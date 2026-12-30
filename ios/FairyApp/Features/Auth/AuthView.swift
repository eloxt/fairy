import FairyCore
import SwiftUI

/// Minimalist authentication screen (Sign In / Sign Up / Reset Password) aligned 1:1 with
/// `fairy-ios-ui-spec-v2-0.md`. Hides server URL completely in Release builds (`#if DEBUG`
/// 3-second long press on top brand mark opens a debug override sheet).
public struct AuthView: View {
    public enum Mode: Equatable, Hashable {
        case login
        case register
        case resetPassword
    }

    @ObservedObject var session: AppSessionController
    @State private var mode: Mode = .login
    @State private var email: String = ""
    @State private var nickname: String = ""
    @State private var password: String = ""
    @State private var confirmPassword: String = ""
    @State private var resetCode: String = ""
    @State private var isSubmitting = false
    @State private var errorMessage: String?
    @State private var infoMessage: String?

    #if DEBUG
    @State private var showDebugServerSheet = false
    @State private var debugServerURLDraft: String = ""
    #endif

    public init(session: AppSessionController) {
        self.session = session
    }

    private var localeCode: String {
        session.resolvedBundleCode
    }

    private var contextualTitle: String {
        switch mode {
        case .login:
            return FairyL10n.string("auth.sign_in.title", locale: localeCode)
        case .register:
            return FairyL10n.string("auth.sign_up.title", locale: localeCode)
        case .resetPassword:
            return FairyL10n.string("auth.reset_password.title", locale: localeCode)
        }
    }

    private var primaryButtonTitle: String {
        switch mode {
        case .login:
            return FairyL10n.string("auth.sign_in.action", locale: localeCode)
        case .register:
            return FairyL10n.string("auth.sign_up.action", locale: localeCode)
        case .resetPassword:
            return FairyL10n.string("auth.reset_password.action", locale: localeCode)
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
            return FairyL10n.string("auth.validation.password_length", locale: localeCode)
        }
        if !confirmPassword.isEmpty && confirmPassword != password {
            return FairyL10n.string("auth.validation.password_mismatch", locale: localeCode)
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
            MonochromeTokens.surfaceCanvas
                .ignoresSafeArea()

            VStack(spacing: 0) {
                topNavigationRow

                ScrollView(showsIndicators: false) {
                    VStack(spacing: 0) {
                        brandHeader
                            .padding(.top, mode == .login ? 48 : 20)
                            .padding(.bottom, 28)

                        VStack(spacing: 12) {
                            inputField(
                                FairyL10n.string("auth.email", locale: localeCode),
                                text: $email,
                                keyboard: .emailAddress,
                                textContentType: .emailAddress
                            )

                            if mode == .register {
                                inputField(
                                    FairyL10n.string("auth.nickname", locale: localeCode),
                                    text: $nickname,
                                    keyboard: .default,
                                    textContentType: .nickname
                                )
                            }

                            if mode == .resetPassword {
                                resetCodeField
                            }

                            PasswordInputField(
                                placeholder: FairyL10n.string(
                                    mode == .resetPassword ? "auth.new_password" : "auth.password",
                                    locale: localeCode
                                ),
                                text: $password,
                                textContentType: mode == .login ? .password : .newPassword,
                                localeCode: localeCode
                            )

                            if mode == .register || mode == .resetPassword {
                                PasswordInputField(
                                    placeholder: FairyL10n.string(
                                        mode == .resetPassword ? "auth.confirm_new_password" : "auth.confirm_password",
                                        locale: localeCode
                                    ),
                                    text: $confirmPassword,
                                    textContentType: .newPassword,
                                    localeCode: localeCode
                                )
                            }
                        }

                        if let passwordValidationHint {
                            Text(passwordValidationHint)
                                .font(.system(size: 12.5))
                                .foregroundStyle(MonochromeTokens.semanticDanger)
                                .frame(maxWidth: .infinity, alignment: .leading)
                                .padding(.top, 8)
                        }

                        if let errorMessage {
                            Text(errorMessage)
                                .font(.system(size: 13))
                                .foregroundStyle(MonochromeTokens.semanticDanger)
                                .frame(maxWidth: .infinity, alignment: .leading)
                                .padding(.top, 10)
                        }

                        if let infoMessage {
                            Text(infoMessage)
                                .font(.system(size: 13))
                                .foregroundStyle(MonochromeTokens.semanticSuccess)
                                .frame(maxWidth: .infinity, alignment: .leading)
                                .padding(.top, 10)
                        }

                        Button {
                            Task { await submit() }
                        } label: {
                            HStack(spacing: 8) {
                                if isSubmitting {
                                    ProgressView()
                                        .tint(MonochromeTokens.accentText)
                                }
                                Text(primaryButtonTitle)
                                    .font(.system(size: 15.5, weight: .semibold))
                            }
                            .foregroundStyle(MonochromeTokens.accentText)
                            .frame(maxWidth: .infinity)
                            .frame(height: 48)
                            .background(
                                MonochromeTokens.accentPrimary.opacity(canSubmit ? 1.0 : 0.42),
                                in: RoundedRectangle(cornerRadius: 12, style: .continuous)
                            )
                        }
                        .disabled(isSubmitting || !canSubmit)
                        .padding(.top, 20)

                        if mode == .login {
                            VStack(spacing: 12) {
                                Button {
                                    switchMode(.register)
                                } label: {
                                    Text(FairyL10n.string("auth.link.no_account", locale: localeCode))
                                        .font(.system(size: 14, weight: .medium))
                                        .foregroundStyle(MonochromeTokens.inkSecondary)
                                }

                                Button {
                                    switchMode(.resetPassword)
                                } label: {
                                    Text(FairyL10n.string("auth.link.forgot_password", locale: localeCode))
                                        .font(.system(size: 14, weight: .medium))
                                        .foregroundStyle(MonochromeTokens.inkMuted)
                                }
                            }
                            .padding(.top, 22)
                        }
                    }
                    .frame(maxWidth: 360)
                    .padding(.horizontal, 24)
                    .padding(.bottom, 32)
                    .frame(maxWidth: .infinity)
                }
                .scrollDismissesKeyboard(.interactively)
            }
        }
        #if DEBUG
        .sheet(isPresented: $showDebugServerSheet) {
            debugServerURLSheet
        }
        #endif
    }

    @ViewBuilder
    private var topNavigationRow: some View {
        HStack {
            if mode != .login {
                Button {
                    switchMode(.login)
                } label: {
                    HStack(spacing: 5) {
                        Image(systemName: "chevron.left")
                            .font(.system(size: 14, weight: .semibold))
                        Text(FairyL10n.string("auth.back_to_sign_in", locale: localeCode))
                            .font(.system(size: 15, weight: .medium))
                    }
                    .foregroundStyle(MonochromeTokens.inkSecondary)
                    .frame(minHeight: 44)
                    .contentShape(Rectangle())
                }
            }
            Spacer(minLength: 0)
        }
        .padding(.horizontal, 20)
        .frame(height: 44)
    }

    private var brandHeader: some View {
        VStack(spacing: 16) {
            #if DEBUG
            FairyBrandMarkView(size: 56, cornerRadius: 14)
                .onLongPressGesture(minimumDuration: 3.0) {
                    FairyHaptics.medium()
                    debugServerURLDraft = session.serverURLString
                    showDebugServerSheet = true
                }
            #else
            FairyBrandMarkView(size: 56, cornerRadius: 14)
            #endif

            Text(contextualTitle)
                .font(.system(size: 24, weight: .semibold))
                .foregroundStyle(MonochromeTokens.inkPrimary)
                .multilineTextAlignment(.center)
        }
    }

    private func inputField(
        _ placeholder: String,
        text: Binding<String>,
        keyboard: UIKeyboardType,
        textContentType: UITextContentType?
    ) -> some View {
        TextField(placeholder, text: text)
            .keyboardType(keyboard)
            .textContentType(textContentType)
            .textInputAutocapitalization(.never)
            .autocorrectionDisabled(true)
            .font(.system(size: 15.5))
            .foregroundStyle(MonochromeTokens.inkPrimary)
            .padding(.horizontal, 14)
            .frame(height: 46)
            .background(
                MonochromeTokens.surfaceElevated,
                in: RoundedRectangle(cornerRadius: 12, style: .continuous)
            )
            .overlay(
                RoundedRectangle(cornerRadius: 12, style: .continuous)
                    .stroke(MonochromeTokens.hairlineDefault, lineWidth: 0.5)
            )
    }

    private var resetCodeField: some View {
        TextField(FairyL10n.string("auth.reset_password.code", locale: localeCode), text: $resetCode)
            .font(.body.monospaced())
            .keyboardType(.asciiCapable)
            .textInputAutocapitalization(.never)
            .autocorrectionDisabled(true)
            .foregroundStyle(MonochromeTokens.inkPrimary)
            .padding(.horizontal, 14)
            .frame(height: 46)
            .background(
                MonochromeTokens.surfaceElevated,
                in: RoundedRectangle(cornerRadius: 12, style: .continuous)
            )
            .overlay(
                RoundedRectangle(cornerRadius: 12, style: .continuous)
                    .stroke(MonochromeTokens.hairlineDefault, lineWidth: 0.5)
            )
    }

    private func switchMode(_ target: Mode) {
        withAnimation(MonochromeTokens.interactiveSpring) {
            mode = target
            errorMessage = nil
            infoMessage = nil
            password = ""
            confirmPassword = ""
            resetCode = ""
        }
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
                FairyHaptics.success()

            case .register:
                let resp = try await session.register(
                    email: trimmedEmail,
                    password: password,
                    nickname: nickname.trimmingCharacters(in: .whitespacesAndNewlines),
                    signupNote: nil
                )
                FairyHaptics.success()
                password = ""
                confirmPassword = ""
                mode = .login
                if resp.user.status == .pending {
                    infoMessage = FairyL10n.string("auth.register.pending_info", locale: localeCode)
                } else {
                    infoMessage = FairyL10n.string("auth.register.success_info", locale: localeCode)
                }

            case .resetPassword:
                try await session.resetPassword(
                    email: trimmedEmail,
                    code: resetCode.trimmingCharacters(in: .whitespacesAndNewlines),
                    newPassword: password
                )
                FairyHaptics.success()
                password = ""
                confirmPassword = ""
                resetCode = ""
                mode = .login
                infoMessage = FairyL10n.string("auth.reset.success_info", locale: localeCode)
            }
        } catch {
            errorMessage = FairyErrorLocalizer.localize(error, locale: localeCode)
            FairyHaptics.error()
        }
    }

    #if DEBUG
    private var debugServerURLSheet: some View {
        NavigationStack {
            Form {
                Section {
                    TextField(AppSessionController.defaultServerURLString, text: $debugServerURLDraft)
                        .keyboardType(.URL)
                        .textInputAutocapitalization(.never)
                        .autocorrectionDisabled(true)
                } footer: {
                    Text(FairyL10n.string("auth.debug.server_hint", locale: localeCode))
                }
            }
            .navigationTitle(FairyL10n.string("auth.debug.server_title", locale: localeCode))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button(FairyL10n.string("common.cancel", locale: localeCode)) {
                        showDebugServerSheet = false
                    }
                }
                ToolbarItem(placement: .confirmationAction) {
                    Button(FairyL10n.string("common.save", locale: localeCode)) {
                        do {
                            _ = try session.updateServerURL(debugServerURLDraft)
                            infoMessage = FairyL10n.string("auth.debug.server_updated", locale: localeCode)
                            errorMessage = nil
                            showDebugServerSheet = false
                            FairyHaptics.success()
                        } catch {
                            errorMessage = FairyErrorLocalizer.localize(error, locale: localeCode)
                            showDebugServerSheet = false
                            FairyHaptics.error()
                        }
                    }
                }
            }
        }
        .presentationDetents([.medium])
    }
    #endif
}

/// Reusable `46pt` height password field with an embedded `44 × 44pt` `eye` / `eye.slash`
/// reveal toggle that preserves focus smoothly across visibility switches.
struct PasswordInputField: View {
    let placeholder: String
    @Binding var text: String
    let textContentType: UITextContentType?
    let localeCode: String

    @State private var isRevealed = false
    @FocusState private var activeField: FieldKind?

    private enum FieldKind: Hashable {
        case secure
        case plain
    }

    var body: some View {
        HStack(spacing: 0) {
            ZStack {
                if isRevealed {
                    TextField(placeholder, text: $text)
                        .textContentType(textContentType)
                        .textInputAutocapitalization(.never)
                        .autocorrectionDisabled(true)
                        .font(.system(size: 15.5))
                        .foregroundStyle(MonochromeTokens.inkPrimary)
                        .focused($activeField, equals: .plain)
                } else {
                    SecureField(placeholder, text: $text)
                        .textContentType(textContentType)
                        .textInputAutocapitalization(.never)
                        .autocorrectionDisabled(true)
                        .font(.system(size: 15.5))
                        .foregroundStyle(MonochromeTokens.inkPrimary)
                        .focused($activeField, equals: .secure)
                }
            }
            .padding(.leading, 14)

            Button {
                let wasFocused = activeField != nil
                isRevealed.toggle()
                if wasFocused {
                    let target: FieldKind = isRevealed ? .plain : .secure
                    DispatchQueue.main.async {
                        activeField = target
                    }
                }
            } label: {
                Image(systemName: isRevealed ? "eye.slash" : "eye")
                    .font(.system(size: 15, weight: .medium))
                    .foregroundStyle(MonochromeTokens.inkMuted)
                    .frame(width: 44, height: 44)
                    .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .accessibilityLabel(
                FairyL10n.string(
                    isRevealed ? "auth.password.hide" : "auth.password.show",
                    locale: localeCode
                )
            )
        }
        .frame(height: 46)
        .background(
            MonochromeTokens.surfaceElevated,
            in: RoundedRectangle(cornerRadius: 12, style: .continuous)
        )
        .overlay(
            RoundedRectangle(cornerRadius: 12, style: .continuous)
                .stroke(MonochromeTokens.hairlineDefault, lineWidth: 0.5)
        )
    }
}
