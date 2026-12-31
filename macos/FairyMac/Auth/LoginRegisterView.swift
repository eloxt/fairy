import AppKit
import FairyCore
import SwiftUI

/// Static obsidian four-leaf dual-eye brand mark (`56x56pt r14`) loaded from `FairyBrandMark.imageset`.
/// Strictly separated from the 3D Metal Bot Avatar.
public struct FairyBrandMarkView: View {
    public let size: CGFloat
    public let cornerRadius: CGFloat

    public init(size: CGFloat = 56, cornerRadius: CGFloat = 14) {
        self.size = size
        self.cornerRadius = cornerRadius
    }

    public var body: some View {
        Image("FairyBrandMark")
            .resizable()
            .interpolation(.high)
            .scaledToFill()
            .frame(width: size, height: size)
            .clipShape(RoundedRectangle(cornerRadius: cornerRadius, style: .continuous))
            .overlay(
                RoundedRectangle(cornerRadius: cornerRadius, style: .continuous)
                    .strokeBorder(FairyTheme.hairlineSubtle, lineWidth: FairyTheme.hairlineWidth)
            )
            .accessibilityHidden(true)
    }
}

/// Subtle top-right appearance & language controls shared across Auth and Gate views
/// so dual-mode and 0-restart bilingual hot switching can be verified immediately.
struct AuthChromeControlsBar: View {
    static let leadingTrafficLightClearance: CGFloat = 78
    static let trailingPadding: CGFloat = 16
    static let barHeight: CGFloat = 44
    /// Aligns 26pt controls with standard non-toolbar traffic lights (center at y = 16.0pt -> 3.0 + 13.0 = 16.0pt).
    static let controlRowTopOffset: CGFloat = 3
    static let controlHeight: CGFloat = 26

    let session: AppSessionController
    var leadingAction: (() -> Void)? = nil
    var leadingTitle: String? = nil

    #if DEBUG
    var onTapDebugServer: (() -> Void)? = nil
    #endif

    private var l10n: LanguageCoordinator {
        session.languageCoordinator
    }

    var body: some View {
        ZStack(alignment: .top) {
            WindowTitlebarDragOverlay()

            HStack(spacing: 8) {
                if let leadingAction, let leadingTitle {
                    Button(action: leadingAction) {
                        HStack(spacing: 4) {
                            Image(systemName: "chevron.left")
                                .font(.system(size: 11, weight: .semibold))
                            Text(leadingTitle)
                                .font(FairyTheme.Typography.caption12Medium)
                        }
                        .foregroundStyle(FairyTheme.inkSecondary)
                        .padding(.horizontal, 8)
                        .frame(height: Self.controlHeight)
                        .contentShape(Rectangle())
                    }
                    .buttonStyle(.plain)
                }

                Spacer(minLength: 0)

                #if DEBUG
                if let onTapDebugServer {
                    Button(action: onTapDebugServer) {
                        HStack(spacing: 4) {
                            Image(systemName: "server.rack")
                                .font(.system(size: 11, weight: .medium))
                            Text(l10n.localized("auth.debug.server_action"))
                                .font(FairyTheme.Typography.caption12Medium)
                        }
                        .foregroundStyle(FairyTheme.inkMuted)
                        .padding(.horizontal, 8)
                        .frame(height: Self.controlHeight)
                        .background(FairyTheme.modalWell, in: RoundedRectangle(cornerRadius: 6, style: .continuous))
                        .overlay(
                            RoundedRectangle(cornerRadius: 6, style: .continuous)
                                .strokeBorder(FairyTheme.hairlineSubtle, lineWidth: FairyTheme.hairlineWidth)
                        )
                    }
                    .buttonStyle(.plain)
                }
                #endif

                Menu {
                    ForEach(FairyAppearancePreference.allCases) { option in
                        Button {
                            session.appearancePreference = option
                        } label: {
                            HStack {
                                Text(l10n.localized(option.localizationKey))
                                if session.appearancePreference == option {
                                    Image(systemName: "checkmark")
                                }
                            }
                        }
                    }
                } label: {
                    Image(systemName: appearanceSymbol)
                        .font(.system(size: 12, weight: .medium))
                        .foregroundStyle(FairyTheme.inkSecondary)
                        .frame(width: Self.controlHeight, height: Self.controlHeight)
                        .background(FairyTheme.modalWell, in: RoundedRectangle(cornerRadius: 6, style: .continuous))
                        .overlay(
                            RoundedRectangle(cornerRadius: 6, style: .continuous)
                                .strokeBorder(FairyTheme.hairlineSubtle, lineWidth: FairyTheme.hairlineWidth)
                        )
                }
                .menuStyle(.borderlessButton)
                .menuIndicator(.hidden)
                .fixedSize()
                .help(l10n.localized("appearance.title"))
                .accessibilityLabel(l10n.localized("appearance.title"))

                Menu {
                    ForEach(FairyLanguagePreference.allCases) { option in
                        Button {
                            l10n.setPreference(option)
                        } label: {
                            HStack {
                                Text(l10n.displayTitle(for: option))
                                if l10n.preference == option {
                                    Image(systemName: "checkmark")
                                }
                            }
                        }
                    }
                } label: {
                    HStack(spacing: 4) {
                        Image(systemName: "globe")
                            .font(.system(size: 11, weight: .medium))
                        Text(l10n.displayTitle(for: l10n.preference))
                            .font(FairyTheme.Typography.caption12Medium)
                            .lineLimit(1)
                    }
                    .foregroundStyle(FairyTheme.inkSecondary)
                    .padding(.horizontal, 8)
                    .frame(height: Self.controlHeight)
                    .background(FairyTheme.modalWell, in: RoundedRectangle(cornerRadius: 6, style: .continuous))
                    .overlay(
                        RoundedRectangle(cornerRadius: 6, style: .continuous)
                            .strokeBorder(FairyTheme.hairlineSubtle, lineWidth: FairyTheme.hairlineWidth)
                    )
                }
                .menuStyle(.borderlessButton)
                .menuIndicator(.hidden)
                .fixedSize()
                .help(l10n.localized("language.title"))
                .accessibilityLabel(l10n.localized("language.title"))
            }
            .padding(.top, Self.controlRowTopOffset)
            .padding(.leading, Self.leadingTrafficLightClearance)
            .padding(.trailing, Self.trailingPadding)
        }
        .frame(height: Self.barHeight)
    }

    private var appearanceSymbol: String {
        switch session.appearancePreference {
        case .system: return "circle.lefthalf.filled"
        case .light: return "sun.max"
        case .dark: return "moon"
        }
    }
}

/// Minimalist authentication screen (Sign In / Sign Up / Reset Password) centered on Layer 2 `surfaceCanvas`.
/// Uses V6.3 `1.5pt` zero-jitter focus rings on all inputs and hides server URL completely in Release builds.
public struct LoginRegisterView: View {
    public enum Mode: Equatable, Hashable {
        case login
        case register
        case resetPassword
    }

    private enum FocusField: Hashable {
        case email
        case nickname
        case resetCode
        case password
        case confirmPassword
    }

    public let session: AppSessionController

    @State private var mode: Mode = .login
    @State private var email: String = ""
    @State private var nickname: String = ""
    @State private var password: String = ""
    @State private var confirmPassword: String = ""
    @State private var resetCode: String = ""
    @State private var isSubmitting: Bool = false
    @State private var errorMessage: String?
    @State private var infoMessage: String?
    @FocusState private var focusedField: FocusField?

    #if DEBUG
    @State private var showDebugServerSheet: Bool = false
    @State private var debugServerURLDraft: String = ""
    @FocusState private var isDebugServerFieldFocused: Bool
    #endif

    public init(session: AppSessionController, initialMode: Mode = .login) {
        self.session = session
        self._mode = State(initialValue: initialMode)
    }

    private var l10n: LanguageCoordinator {
        session.languageCoordinator
    }

    private var contextualTitle: String {
        switch mode {
        case .login:
            return l10n.localized("auth.sign_in.title")
        case .register:
            return l10n.localized("auth.sign_up.title")
        case .resetPassword:
            return l10n.localized("auth.reset_password.title")
        }
    }

    private var primaryButtonTitle: String {
        switch mode {
        case .login:
            return l10n.localized("auth.sign_in.action")
        case .register:
            return l10n.localized("auth.sign_up.action")
        case .resetPassword:
            return l10n.localized("auth.reset_password.action")
        }
    }

    private var isPasswordLengthValid: Bool {
        (8...128).contains(password.count)
    }

    private var isConfirmPasswordMatch: Bool {
        !confirmPassword.isEmpty && confirmPassword == password
    }

    private var passwordValidationHint: String? {
        guard mode != .login else { return nil }
        if !password.isEmpty && !isPasswordLengthValid {
            return l10n.localized("auth.validation.password_length")
        }
        if !confirmPassword.isEmpty && confirmPassword != password {
            return l10n.localized("auth.validation.password_mismatch")
        }
        return nil
    }

    private var canSubmit: Bool {
        let trimmedEmail = email.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmedEmail.isEmpty else { return false }
        switch mode {
        case .login:
            return !password.isEmpty
        case .register:
            return !nickname.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
                && isPasswordLengthValid
                && isConfirmPasswordMatch
        case .resetPassword:
            return !resetCode.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
                && isPasswordLengthValid
                && isConfirmPasswordMatch
        }
    }

    public var body: some View {
        ZStack {
            FairyTheme.surfaceCanvas
                .ignoresSafeArea()

            VStack(spacing: 0) {
                #if DEBUG
                AuthChromeControlsBar(
                    session: session,
                    leadingAction: mode != .login ? { switchMode(.login) } : nil,
                    leadingTitle: mode != .login ? l10n.localized("auth.back_to_sign_in") : nil,
                    onTapDebugServer: {
                        debugServerURLDraft = session.serverURLString
                        showDebugServerSheet = true
                    }
                )
                #else
                AuthChromeControlsBar(
                    session: session,
                    leadingAction: mode != .login ? { switchMode(.login) } : nil,
                    leadingTitle: mode != .login ? l10n.localized("auth.back_to_sign_in") : nil
                )
                #endif

                Spacer(minLength: 16)

                VStack(spacing: 0) {
                    VStack(spacing: 14) {
                        FairyBrandMarkView(size: 56, cornerRadius: 14)

                        Text(contextualTitle)
                            .font(FairyTheme.Typography.title22)
                            .tracking(FairyTheme.Typography.trackingTitle22)
                            .foregroundStyle(FairyTheme.inkPrimary)
                            .multilineTextAlignment(.center)
                    }
                    .padding(.bottom, 26)

                    VStack(spacing: 10) {
                        macTextField(
                            placeholder: l10n.localized("auth.email"),
                            text: $email,
                            field: .email,
                            monospaced: false
                        )

                        if mode == .register {
                            macTextField(
                                placeholder: l10n.localized("auth.nickname"),
                                text: $nickname,
                                field: .nickname,
                                monospaced: false
                            )
                        }

                        if mode == .resetPassword {
                            macTextField(
                                placeholder: l10n.localized("auth.reset_password.code"),
                                text: $resetCode,
                                field: .resetCode,
                                monospaced: true
                            )
                        }

                        FairyPasswordField(
                            placeholder: l10n.localized(
                                mode == .resetPassword ? "auth.new_password" : "auth.password"
                            ),
                            text: $password,
                            isError: mode != .login && !password.isEmpty && !isPasswordLengthValid,
                            showLabel: l10n.localized("auth.password.show"),
                            hideLabel: l10n.localized("auth.password.hide"),
                            onSubmit: {
                                if canSubmit && !isSubmitting {
                                    Task { await submit() }
                                }
                            }
                        )

                        if mode == .register || mode == .resetPassword {
                            FairyPasswordField(
                                placeholder: l10n.localized(
                                    mode == .resetPassword ? "auth.confirm_new_password" : "auth.confirm_password"
                                ),
                                text: $confirmPassword,
                                isError: !confirmPassword.isEmpty && !isConfirmPasswordMatch,
                                showLabel: l10n.localized("auth.password.show"),
                                hideLabel: l10n.localized("auth.password.hide"),
                                onSubmit: {
                                    if canSubmit && !isSubmitting {
                                        Task { await submit() }
                                    }
                                }
                            )
                        }
                    }

                    if let passwordValidationHint {
                        Text(passwordValidationHint)
                            .font(FairyTheme.Typography.caption12)
                            .foregroundStyle(FairyTheme.semanticDanger)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .padding(.top, 8)
                    }

                    if let errorMessage {
                        Text(errorMessage)
                            .font(FairyTheme.Typography.caption12)
                            .foregroundStyle(FairyTheme.semanticDanger)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .padding(.top, 8)
                    }

                    if let infoMessage {
                        Text(infoMessage)
                            .font(FairyTheme.Typography.caption12)
                            .foregroundStyle(FairyTheme.semanticSuccess)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .padding(.top, 8)
                    }

                    let isActionEnabled = canSubmit && !isSubmitting
                    // Preserve native `.disabled(!isActionEnabled)` for AXEnabled == false and keyboard
                    // Tab skipping while `AuthPrimaryButtonStyle` renders our monochrome disabled palette
                    // at full WCAG AA contrast without AppKit/SwiftUI double-dimming.
                    Button {
                        guard isActionEnabled else { return }
                        Task { await submit() }
                    } label: {
                        HStack(spacing: 8) {
                            if isSubmitting {
                                ProgressView()
                                    .controlSize(.small)
                            }
                            Text(primaryButtonTitle)
                                .font(FairyTheme.Typography.body14)
                        }
                        .foregroundStyle(isActionEnabled ? FairyTheme.accentText : FairyTheme.disabledButtonForeground)
                        .frame(maxWidth: .infinity)
                        .frame(height: FairyTheme.Metrics.authInputHeight)
                        .background(
                            isActionEnabled ? FairyTheme.accentPrimary : FairyTheme.disabledButtonBackground,
                            in: RoundedRectangle(
                                cornerRadius: FairyTheme.Metrics.authInputRadius,
                                style: .continuous
                            )
                        )
                        .overlay(
                            RoundedRectangle(
                                cornerRadius: FairyTheme.Metrics.authInputRadius,
                                style: .continuous
                            )
                            .strokeBorder(
                                isActionEnabled ? Color.clear : FairyTheme.hairlineDefault,
                                lineWidth: FairyTheme.hairlineWidth
                            )
                        )
                    }
                    .buttonStyle(AuthPrimaryButtonStyle())
                    .disabled(!isActionEnabled)
                    .accessibilityLabel(primaryButtonTitle)
                    .padding(.top, 16)

                    if mode == .login {
                        VStack(spacing: 8) {
                            Button {
                                switchMode(.register)
                            } label: {
                                Text(l10n.localized("auth.link.no_account"))
                                    .font(FairyTheme.Typography.body13Medium)
                                    .foregroundStyle(FairyTheme.inkSecondary)
                            }
                            .buttonStyle(.plain)

                            Button {
                                switchMode(.resetPassword)
                            } label: {
                                Text(l10n.localized("auth.link.forgot_password"))
                                    .font(FairyTheme.Typography.caption12)
                                    .foregroundStyle(FairyTheme.inkMuted)
                            }
                            .buttonStyle(.plain)
                        }
                        .padding(.top, 18)
                    }
                }
                .frame(maxWidth: 320)
                .padding(.horizontal, 24)

                Spacer(minLength: 28)
            }
        }
        #if DEBUG
        .sheet(isPresented: $showDebugServerSheet) {
            debugServerSheet
        }
        #endif
    }

    private func macTextField(
        placeholder: String,
        text: Binding<String>,
        field: FocusField,
        monospaced: Bool
    ) -> some View {
        let isFocused = focusedField == field
        return TextField(placeholder, text: text)
            .textFieldStyle(.plain)
            .focusEffectDisabled()
            .font(monospaced ? FairyTheme.Typography.codeMono : FairyTheme.Typography.body13)
            .foregroundStyle(FairyTheme.inkPrimary)
            .focused($focusedField, equals: field)
            .onSubmit {
                if canSubmit && !isSubmitting {
                    Task { await submit() }
                }
            }
            .padding(.horizontal, 12)
            .frame(height: FairyTheme.Metrics.authInputHeight)
            .background(
                FairyTheme.surfaceElevated,
                in: RoundedRectangle(cornerRadius: FairyTheme.Metrics.authInputRadius, style: .continuous)
            )
            .overlay(
                RoundedRectangle(cornerRadius: FairyTheme.Metrics.authInputRadius, style: .continuous)
                    .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
            )
            .fairyFocusRing(
                isFocused: isFocused,
                cornerRadius: FairyTheme.Metrics.authInputRadius
            )
    }

    private func switchMode(_ target: Mode) {
        mode = target
        errorMessage = nil
        infoMessage = nil
        password = ""
        confirmPassword = ""
        resetCode = ""
    }

    private func submit() async {
        errorMessage = nil
        infoMessage = nil
        isSubmitting = true
        defer { isSubmitting = false }

        let trimmedEmail = email.trimmingCharacters(in: .whitespacesAndNewlines)
        do {
            switch mode {
            case .login:
                try await session.login(email: trimmedEmail, password: password)

            case .register:
                let resp = try await session.register(
                    email: trimmedEmail,
                    password: password,
                    nickname: nickname.trimmingCharacters(in: .whitespacesAndNewlines),
                    signupNote: nil
                )
                password = ""
                confirmPassword = ""
                if resp.user.status != .pending {
                    mode = .login
                    infoMessage = l10n.localized("auth.register.success_info")
                }

            case .resetPassword:
                try await session.resetPassword(
                    email: trimmedEmail,
                    code: resetCode.trimmingCharacters(in: .whitespacesAndNewlines),
                    newPassword: password
                )
                password = ""
                confirmPassword = ""
                resetCode = ""
                mode = .login
                infoMessage = l10n.localized("auth.reset.success_info")
            }
        } catch {
            errorMessage = session.localizedError(error)
        }
    }

    #if DEBUG
    private var debugServerSheet: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text(l10n.localized("auth.debug.server_title"))
                .font(FairyTheme.Typography.heading17)
                .foregroundStyle(FairyTheme.inkPrimary)

            TextField(AppSessionController.defaultServerURLString, text: $debugServerURLDraft)
                .textFieldStyle(.plain)
                .focusEffectDisabled()
                .font(FairyTheme.Typography.codeMono)
                .foregroundStyle(FairyTheme.inkPrimary)
                .focused($isDebugServerFieldFocused)
                .padding(.horizontal, 12)
                .frame(height: FairyTheme.Metrics.authInputHeight)
                .background(
                    FairyTheme.surfaceElevated,
                    in: RoundedRectangle(cornerRadius: FairyTheme.Metrics.authInputRadius, style: .continuous)
                )
                .overlay(
                    RoundedRectangle(cornerRadius: FairyTheme.Metrics.authInputRadius, style: .continuous)
                        .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
                )
                .fairyFocusRing(
                    isFocused: isDebugServerFieldFocused,
                    cornerRadius: FairyTheme.Metrics.authInputRadius
                )

            Text(l10n.localized("auth.debug.server_hint"))
                .font(FairyTheme.Typography.caption12)
                .foregroundStyle(FairyTheme.inkMuted)

            HStack {
                Spacer()
                Button(l10n.localized("common.cancel")) {
                    showDebugServerSheet = false
                }
                .keyboardShortcut(.cancelAction)

                Button(l10n.localized("common.save")) {
                    do {
                        _ = try session.updateServerURL(debugServerURLDraft)
                        infoMessage = l10n.localized("auth.debug.server_updated")
                        errorMessage = nil
                        showDebugServerSheet = false
                    } catch {
                        errorMessage = session.localizedError(error)
                        showDebugServerSheet = false
                    }
                }
                .keyboardShortcut(.defaultAction)
            }
        }
        .padding(20)
        .frame(width: 400)
        .background(FairyTheme.surfaceCanvas)
    }
    #endif
}

/// Zero-dimming primary button style so native `.disabled(true)` keeps `AXEnabled == false`
/// and keyboard Tab skipping without washing out our high-contrast monochrome disabled tokens.
struct AuthPrimaryButtonStyle: ButtonStyle {
    func makeBody(configuration: Configuration) -> some View {
        configuration.label
            .opacity(configuration.isPressed ? 0.88 : 1.0)
    }
}

/// `36pt r8` macOS password field with V6.3 `1.5pt` zero-jitter focus ring and embedded eye toggle.
public struct FairyPasswordField: View {
    public let placeholder: String
    @Binding public var text: String
    public let isError: Bool
    public let showLabel: String
    public let hideLabel: String
    public let onSubmit: () -> Void

    @State private var isRevealed: Bool = false
    @FocusState private var activeKind: FieldKind?

    private enum FieldKind: Hashable {
        case secure
        case plain
    }

    public init(
        placeholder: String,
        text: Binding<String>,
        isError: Bool = false,
        showLabel: String,
        hideLabel: String,
        onSubmit: @escaping () -> Void = {}
    ) {
        self.placeholder = placeholder
        self._text = text
        self.isError = isError
        self.showLabel = showLabel
        self.hideLabel = hideLabel
        self.onSubmit = onSubmit
    }

    public var body: some View {
        HStack(spacing: 0) {
            ZStack {
                if isRevealed {
                    TextField(placeholder, text: $text)
                        .textFieldStyle(.plain)
                        .focusEffectDisabled()
                        .font(FairyTheme.Typography.body13)
                        .foregroundStyle(FairyTheme.inkPrimary)
                        .focused($activeKind, equals: .plain)
                        .onSubmit(onSubmit)
                } else {
                    SecureField(placeholder, text: $text)
                        .textFieldStyle(.plain)
                        .focusEffectDisabled()
                        .font(FairyTheme.Typography.body13)
                        .foregroundStyle(FairyTheme.inkPrimary)
                        .focused($activeKind, equals: .secure)
                        .onSubmit(onSubmit)
                }
            }
            .padding(.leading, 12)

            Button {
                let wasFocused = activeKind != nil
                isRevealed.toggle()
                if wasFocused {
                    let next: FieldKind = isRevealed ? .plain : .secure
                    DispatchQueue.main.async {
                        activeKind = next
                    }
                }
            } label: {
                Image(systemName: isRevealed ? "eye.slash" : "eye")
                    .font(.system(size: 13, weight: .medium))
                    .foregroundStyle(FairyTheme.inkMuted)
                    .frame(width: 34, height: FairyTheme.Metrics.authInputHeight)
                    .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .accessibilityLabel(isRevealed ? hideLabel : showLabel)
        }
        .frame(height: FairyTheme.Metrics.authInputHeight)
        .background(
            FairyTheme.surfaceElevated,
            in: RoundedRectangle(cornerRadius: FairyTheme.Metrics.authInputRadius, style: .continuous)
        )
        .overlay(
            RoundedRectangle(cornerRadius: FairyTheme.Metrics.authInputRadius, style: .continuous)
                .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
        )
        .fairyFocusRing(
            isFocused: activeKind != nil,
            cornerRadius: FairyTheme.Metrics.authInputRadius,
            isError: isError
        )
    }
}
