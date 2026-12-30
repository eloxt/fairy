import FairyCore
import SwiftUI

/// Login, Register, and Reset Password view laid directly on `surfaceCanvas` with zero heavy outer card.
/// Strictly does NOT trigger push notification permission requests on this screen.
public struct AuthView: View {
    public enum AuthMode: String, CaseIterable, Identifiable {
        case login = "登录"
        case register = "注册"
        case resetPassword = "重置密码"
        public var id: String { rawValue }
    }

    @ObservedObject public var session: AppSessionController

    @State private var mode: AuthMode = .login
    @State private var email = ""
    @State private var password = ""
    @State private var nickname = ""
    @State private var signupNote = ""
    @State private var resetCode = ""
    @State private var showServerConfig = false
    @State private var serverURLDraft = ""
    @State private var isSubmitting = false
    @State private var errorMessage: String?
    @State private var infoMessage: String?

    public init(session: AppSessionController) {
        self.session = session
    }

    public var body: some View {
        ScrollView {
            VStack(spacing: 24) {
                headerBrand
                    .padding(.top, 44)

                Picker("模式", selection: $mode) {
                    ForEach(AuthMode.allCases) { m in
                        Text(m.rawValue).tag(m)
                    }
                }
                .pickerStyle(.segmented)

                formFields

                if let errorMessage {
                    Text(errorMessage)
                        .font(.system(size: 13))
                        .foregroundStyle(MonochromeTokens.semanticDanger)
                        .frame(maxWidth: .infinity, alignment: .leading)
                }

                if let infoMessage {
                    Text(infoMessage)
                        .font(.system(size: 13))
                        .foregroundStyle(MonochromeTokens.semanticSuccess)
                        .frame(maxWidth: .infinity, alignment: .leading)
                }

                Button {
                    submitAction()
                } label: {
                    HStack(spacing: 8) {
                        if isSubmitting {
                            ProgressView()
                                .tint(MonochromeTokens.accentText)
                                .controlSize(.small)
                        }
                        Text(submitTitle)
                            .font(.system(size: 16, weight: .semibold))
                            .foregroundStyle(MonochromeTokens.accentText)
                    }
                    .frame(maxWidth: .infinity)
                    .frame(height: 48)
                    .background(
                        canSubmit ? MonochromeTokens.accentPrimary : MonochromeTokens.inkMuted.opacity(0.4),
                        in: RoundedRectangle(cornerRadius: 12, style: .continuous)
                    )
                }
                .buttonStyle(FairyPressableButtonStyle())
                .disabled(!canSubmit || isSubmitting)

                serverURLDisclosure
                    .padding(.top, 6)
            }
            .padding(.horizontal, 24)
            .padding(.bottom, 32)
            .frame(maxWidth: 440)
            .frame(maxWidth: .infinity)
        }
        .scrollDismissesKeyboard(.interactively)
        .background(MonochromeTokens.surfaceCanvas.ignoresSafeArea())
        .onAppear {
            serverURLDraft = session.serverURLString
        }
        .onChange(of: mode) { _, _ in
            errorMessage = nil
            infoMessage = nil
        }
    }

    private var headerBrand: some View {
        VStack(spacing: 12) {
            BotAvatarView(
                shape: .clover,
                color: .graphite,
                size: 64,
                canvasSize: 76,
                slot: .hero(radius: 100)
            )
            Text("Fairy")
                .font(.system(size: 22, weight: .semibold))
                .foregroundStyle(MonochromeTokens.inkPrimary)
            Text("个人 AI 助手工作台")
                .font(.system(size: 14))
                .foregroundStyle(MonochromeTokens.inkMuted)
        }
    }

    private var formFields: some View {
        VStack(spacing: 12) {
            inputField("邮箱", text: $email, keyboard: .emailAddress, isSecure: false)

            if mode == .register {
                inputField("昵称", text: $nickname, keyboard: .default, isSecure: false)
            }

            if mode == .resetPassword {
                inputField("重置验证码", text: $resetCode, keyboard: .asciiCapable, isSecure: false)
            }

            inputField(
                mode == .resetPassword ? "新密码" : "密码",
                text: $password,
                keyboard: .default,
                isSecure: true
            )

            if mode == .register {
                inputField("申请说明（可选）", text: $signupNote, keyboard: .default, isSecure: false)
            }
        }
    }

    @ViewBuilder
    private func inputField(
        _ placeholder: String,
        text: Binding<String>,
        keyboard: UIKeyboardType,
        isSecure: Bool
    ) -> some View {
        Group {
            if isSecure {
                SecureField(placeholder, text: text)
                    .textContentType(mode == .login ? .password : .newPassword)
            } else {
                TextField(placeholder, text: text)
                    .keyboardType(keyboard)
                    .textInputAutocapitalization(.never)
                    .autocorrectionDisabled(true)
                    .textContentType(keyboard == .emailAddress ? .emailAddress : .none)
            }
        }
        .font(.system(size: 15.5))
        .foregroundStyle(MonochromeTokens.inkPrimary)
        .padding(.horizontal, 14)
        .frame(height: 46)
        .background(
            RoundedRectangle(cornerRadius: 12, style: .continuous)
                .fill(MonochromeTokens.surfaceGrouped)
        )
        .overlay(
            RoundedRectangle(cornerRadius: 12, style: .continuous)
                .strokeBorder(MonochromeTokens.hairlineDefault, lineWidth: MonochromeTokens.hairlineWidth)
        )
    }

    private var serverURLDisclosure: some View {
        VStack(alignment: .leading, spacing: 10) {
            Button {
                FairyHaptics.selection()
                withAnimation(MonochromeTokens.interactiveSpring) {
                    showServerConfig.toggle()
                }
            } label: {
                HStack(spacing: 6) {
                    Image(systemName: "server.rack")
                        .font(.system(size: 12.5))
                    Text("服务器地址")
                        .font(.system(size: 13, weight: .medium))
                    Spacer()
                    Text(session.serverURLString)
                        .font(.system(size: 12))
                        .foregroundStyle(MonochromeTokens.inkMuted)
                        .lineLimit(1)
                    Image(systemName: showServerConfig ? "chevron.up" : "chevron.down")
                        .font(.system(size: 11, weight: .semibold))
                }
                .foregroundStyle(MonochromeTokens.inkSecondary)
                .padding(.vertical, 8)
            }
            .buttonStyle(.plain)

            if showServerConfig {
                VStack(alignment: .leading, spacing: 8) {
                    TextField("https://your-fairy-server.example.com", text: $serverURLDraft)
                        .keyboardType(.URL)
                        .textInputAutocapitalization(.never)
                        .autocorrectionDisabled(true)
                        .font(.system(size: 14, design: .monospaced))
                        .padding(.horizontal, 12)
                        .frame(height: 44)
                        .background(
                            RoundedRectangle(cornerRadius: 12, style: .continuous)
                                .fill(MonochromeTokens.surfaceGrouped)
                        )
                        .overlay(
                            RoundedRectangle(cornerRadius: 12, style: .continuous)
                                .strokeBorder(MonochromeTokens.hairlineDefault, lineWidth: MonochromeTokens.hairlineWidth)
                        )

                    HStack {
                        Text("远程地址必须使用 HTTPS；仅本地开发支持 localhost HTTP")
                            .font(.system(size: 11.5))
                            .foregroundStyle(MonochromeTokens.inkMuted)
                        Spacer()
                        Button("保存") {
                            applyServerURL()
                        }
                        .font(.system(size: 13, weight: .semibold))
                        .foregroundStyle(MonochromeTokens.inkPrimary)
                    }
                }
            }
        }
    }

    private var submitTitle: String {
        switch mode {
        case .login: return "登录"
        case .register: return "提交注册"
        case .resetPassword: return "重置密码"
        }
    }

    private var canSubmit: Bool {
        let trimmedEmail = email.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmedEmail.isEmpty, !password.isEmpty else { return false }
        switch mode {
        case .login: return true
        case .register: return !nickname.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        case .resetPassword: return !resetCode.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        }
    }

    private func applyServerURL() {
        do {
            let normalized = try session.updateServerURL(serverURLDraft)
            serverURLDraft = normalized.absoluteString
            errorMessage = nil
            infoMessage = "已更新服务器地址"
            FairyHaptics.success()
        } catch {
            errorMessage = "服务器地址无效：\(error.localizedDescription)"
            FairyHaptics.error()
        }
    }

    private func submitAction() {
        errorMessage = nil
        infoMessage = nil
        let trimmedEmail = email.trimmingCharacters(in: .whitespacesAndNewlines)
        let trimmedURL = serverURLDraft.trimmingCharacters(in: .whitespacesAndNewlines)
        if !trimmedURL.isEmpty && trimmedURL != session.serverURLString {
            do {
                _ = try session.updateServerURL(trimmedURL)
            } catch {
                errorMessage = "服务器地址无效：\(error.localizedDescription)"
                return
            }
        }

        isSubmitting = true
        Task {
            defer { isSubmitting = false }
            do {
                switch mode {
                case .login:
                    try await session.login(email: trimmedEmail, password: password)
                    FairyHaptics.success()

                case .register:
                    let trimmedNote = signupNote.trimmingCharacters(in: .whitespacesAndNewlines)
                    let resp = try await session.register(
                        email: trimmedEmail,
                        password: password,
                        nickname: nickname.trimmingCharacters(in: .whitespacesAndNewlines),
                        signupNote: trimmedNote.isEmpty ? nil : trimmedNote
                    )
                    FairyHaptics.success()
                    if resp.user.status == .pending {
                        infoMessage = "注册已提交，等待审核通过后即可登录。"
                    } else {
                        infoMessage = "注册成功，请登录。"
                        mode = .login
                    }

                case .resetPassword:
                    try await session.resetPassword(
                        email: trimmedEmail,
                        code: resetCode.trimmingCharacters(in: .whitespacesAndNewlines),
                        newPassword: password
                    )
                    FairyHaptics.success()
                    infoMessage = "密码已重置，请使用新密码登录。"
                    password = ""
                    resetCode = ""
                    mode = .login
                }
            } catch {
                FairyHaptics.error()
                errorMessage = error.localizedDescription
            }
        }
    }
}
