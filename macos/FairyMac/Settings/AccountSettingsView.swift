import AppKit
import FairyCore
import SwiftUI
import UniformTypeIdentifiers

public enum AccountAvatarLoadError: Error, Equatable, Sendable {
    case emptyFile
    case exceedsMaxSize(byteCount: Int, maxBytes: Int)
    case unreadable
}

/// Off-main-actor avatar file loader enforcing the strict `2 MiB` (`2,097,152` bytes) upload limit
/// before and after reading file bytes from disk.
public enum AccountAvatarFileLoader: Sendable {
    public static let maxAvatarBytes: Int = 2 * 1024 * 1024

    public struct LoadedAvatar: Sendable, Equatable {
        public let data: Data
        public let contentType: String
    }

    public static func load(from url: URL) async throws -> LoadedAvatar {
        try await Task.detached(priority: .userInitiated) {
            if let values = try? url.resourceValues(forKeys: [.fileSizeKey]),
               let fileSize = values.fileSize,
               fileSize > maxAvatarBytes {
                throw AccountAvatarLoadError.exceedsMaxSize(byteCount: fileSize, maxBytes: maxAvatarBytes)
            }
            guard let data = try? Data(contentsOf: url) else {
                throw AccountAvatarLoadError.unreadable
            }
            guard !data.isEmpty else {
                throw AccountAvatarLoadError.emptyFile
            }
            if data.count > maxAvatarBytes {
                throw AccountAvatarLoadError.exceedsMaxSize(byteCount: data.count, maxBytes: maxAvatarBytes)
            }
            let mime: String
            switch url.pathExtension.lowercased() {
            case "jpg", "jpeg": mime = "image/jpeg"
            case "webp": mime = "image/webp"
            default: mime = "image/png"
            }
            return LoadedAvatar(data: data, contentType: mime)
        }.value
    }
}

/// Tab 2 of Settings: Account (profile avatar upload/remove, nickname/email/role,
/// Change Password 8-128 chars with show/hide eye buttons, Sign Out This Device / All Devices).
public struct AccountSettingsView: View {
    public let session: AppSessionController
    public let onConfirmSignOut: (Bool) -> Void

    @State private var currentPassword: String = ""
    @State private var newPassword: String = ""
    @State private var confirmPassword: String = ""
    @State private var showCurrentPassword: Bool = false
    @State private var showNewPassword: Bool = false
    @State private var showConfirmPassword: Bool = false
    @State private var isUploadingAvatar: Bool = false
    @State private var isChangingPassword: Bool = false
    @State private var statusMessage: String?
    @State private var errorMessage: String?
    @FocusState private var focusedField: PasswordField?

    private enum PasswordField: Hashable {
        case current, new, confirm
    }

    public init(
        session: AppSessionController,
        onConfirmSignOut: @escaping (Bool) -> Void
    ) {
        self.session = session
        self.onConfirmSignOut = onConfirmSignOut
    }

    private var l10n: LanguageCoordinator {
        session.languageCoordinator
    }

    public var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            if let statusMessage, !statusMessage.isEmpty {
                Text(statusMessage)
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.semanticSuccess)
                    .padding(10)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background(FairyTheme.semanticSuccessSoft, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
            }

            if let errorMessage, !errorMessage.isEmpty {
                Text(errorMessage)
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.semanticDanger)
                    .padding(10)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background(FairyTheme.semanticDangerSoft, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
            }

            // Card 1: Profile & Avatar
            settingsCard {
                HStack(spacing: 16) {
                    avatarPreview

                    VStack(alignment: .leading, spacing: 4) {
                        HStack(spacing: 6) {
                            Text(displayName)
                                .font(FairyTheme.Typography.subhead15)
                                .foregroundStyle(FairyTheme.inkPrimary)

                            if let role = session.currentUser?.role {
                                Text(roleDisplayName(role))
                                    .font(FairyTheme.Typography.micro11)
                                    .foregroundStyle(FairyTheme.inkSecondary)
                                    .padding(.horizontal, 7)
                                    .padding(.vertical, 2)
                                    .background(FairyTheme.modalWell, in: Capsule())
                            }
                        }

                        if let email = session.currentUser?.email {
                            Text(email)
                                .font(FairyTheme.Typography.caption12)
                                .foregroundStyle(FairyTheme.inkMuted)
                        }

                        HStack(spacing: 8) {
                            Button(l10n.localized("settings.account.upload_avatar")) {
                                pickAndUploadAvatar()
                            }
                            .buttonStyle(.bordered)
                            .controlSize(.small)
                            .disabled(isUploadingAvatar)

                            if session.userAvatarStore.avatarImage != nil || (session.currentUser?.avatarURL?.isEmpty == false) {
                                Button(l10n.localized("settings.account.remove_avatar")) {
                                    removeAvatar()
                                }
                                .buttonStyle(.bordered)
                                .controlSize(.small)
                                .disabled(isUploadingAvatar)
                            }
                        }
                        .padding(.top, 4)
                    }

                    Spacer(minLength: 0)
                }
            }

            // Card 2: Change Password (8-128 chars with Show/Hide)
            settingsCard {
                VStack(alignment: .leading, spacing: 12) {
                    Text(l10n.localized("settings.account.change_password_title"))
                        .font(FairyTheme.Typography.body14)
                        .foregroundStyle(FairyTheme.inkPrimary)

                    passwordFieldRow(
                        label: l10n.localized("settings.account.current_password"),
                        text: $currentPassword,
                        isRevealed: $showCurrentPassword,
                        field: .current
                    )

                    passwordFieldRow(
                        label: l10n.localized("settings.account.new_password"),
                        text: $newPassword,
                        isRevealed: $showNewPassword,
                        field: .new
                    )

                    passwordFieldRow(
                        label: l10n.localized("settings.account.confirm_password"),
                        text: $confirmPassword,
                        isRevealed: $showConfirmPassword,
                        field: .confirm
                    )

                    HStack {
                        Text(l10n.localized("settings.account.password_hint"))
                            .font(FairyTheme.Typography.micro11)
                            .foregroundStyle(FairyTheme.inkMuted)

                        Spacer(minLength: 0)

                        Button {
                            submitPasswordChange()
                        } label: {
                            Text(l10n.localized("settings.account.update_password_action"))
                                .font(FairyTheme.Typography.caption12Medium)
                                .foregroundStyle(FairyTheme.accentText)
                                .padding(.horizontal, 14)
                                .frame(height: 30)
                                .background(
                                    FairyTheme.accentPrimary.opacity(canSubmitPassword ? 1.0 : 0.4),
                                    in: RoundedRectangle(cornerRadius: 7, style: .continuous)
                                )
                        }
                        .buttonStyle(.plain)
                        .disabled(!canSubmitPassword || isChangingPassword)
                    }
                }
            }

            // Card 3: Sessions & Sign Out
            settingsCard {
                VStack(alignment: .leading, spacing: 10) {
                    Text(l10n.localized("settings.account.sessions_title"))
                        .font(FairyTheme.Typography.body14)
                        .foregroundStyle(FairyTheme.inkPrimary)

                    HStack(spacing: 10) {
                        Button {
                            onConfirmSignOut(false)
                        } label: {
                            Text(l10n.localized("settings.account.sign_out_device"))
                                .font(FairyTheme.Typography.body13Medium)
                                .foregroundStyle(FairyTheme.inkPrimary)
                                .padding(.horizontal, 14)
                                .frame(height: 30)
                                .background(FairyTheme.surfaceCanvas, in: RoundedRectangle(cornerRadius: 7, style: .continuous))
                                .overlay(
                                    RoundedRectangle(cornerRadius: 7, style: .continuous)
                                        .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
                                )
                        }
                        .buttonStyle(.plain)

                        Button {
                            onConfirmSignOut(true)
                        } label: {
                            Text(l10n.localized("settings.account.sign_out_all"))
                                .font(FairyTheme.Typography.body13Medium)
                                .foregroundStyle(FairyTheme.semanticDanger)
                                .padding(.horizontal, 14)
                                .frame(height: 30)
                                .background(FairyTheme.semanticDangerSoft, in: RoundedRectangle(cornerRadius: 7, style: .continuous))
                        }
                        .buttonStyle(.plain)
                    }
                }
            }
        }
        .task {
            await session.userAvatarStore.refreshIfNeeded(session: session)
        }
    }

    private var avatarPreview: some View {
        let initial = String(displayName.prefix(1)).uppercased()
        return Group {
            if let img = session.userAvatarStore.avatarImage {
                Image(nsImage: img)
                    .resizable()
                    .scaledToFill()
                    .frame(width: 56, height: 56)
                    .clipShape(Circle())
                    .overlay(Circle().strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth))
            } else {
                Circle()
                    .fill(FairyTheme.accentPrimary)
                    .frame(width: 56, height: 56)
                    .overlay(
                        Text(initial.isEmpty ? "F" : initial)
                            .font(.system(size: 22, weight: .semibold))
                            .foregroundStyle(FairyTheme.accentText)
                    )
            }
        }
    }

    private var displayName: String {
        if let nick = session.currentUser?.nickname.trimmingCharacters(in: .whitespacesAndNewlines), !nick.isEmpty {
            return nick
        }
        return session.currentUser?.email ?? l10n.localized("app.name")
    }

    private func roleDisplayName(_ role: UserRole) -> String {
        switch role {
        case .owner: return l10n.localized("settings.account.role.owner")
        case .admin: return l10n.localized("settings.account.role.admin")
        case .user: return l10n.localized("settings.account.role.user")
        case .unknown(let raw): return raw
        }
    }

    private func passwordFieldRow(
        label: String,
        text: Binding<String>,
        isRevealed: Binding<Bool>,
        field: PasswordField
    ) -> some View {
        VStack(alignment: .leading, spacing: 5) {
            Text(label)
                .font(FairyTheme.Typography.caption12Medium)
                .foregroundStyle(FairyTheme.inkSecondary)

            HStack(spacing: 6) {
                if isRevealed.wrappedValue {
                    TextField("", text: text)
                        .textFieldStyle(.plain)
                        .focusEffectDisabled()
                        .font(FairyTheme.Typography.body13)
                        .foregroundStyle(FairyTheme.inkPrimary)
                        .focused($focusedField, equals: field)
                } else {
                    SecureField("", text: text)
                        .textFieldStyle(.plain)
                        .focusEffectDisabled()
                        .font(FairyTheme.Typography.body13)
                        .foregroundStyle(FairyTheme.inkPrimary)
                        .focused($focusedField, equals: field)
                }

                Button {
                    isRevealed.wrappedValue.toggle()
                } label: {
                    Image(systemName: isRevealed.wrappedValue ? "eye.slash" : "eye")
                        .font(.system(size: 12))
                        .foregroundStyle(FairyTheme.inkMuted)
                }
                .buttonStyle(.plain)
            }
            .padding(.horizontal, 10)
            .frame(height: 32)
            .background(FairyTheme.surfaceCanvas, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
            .overlay(
                RoundedRectangle(cornerRadius: 8, style: .continuous)
                    .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
            )
            .fairyFocusRing(isFocused: focusedField == field, cornerRadius: 8)
        }
    }

    private var canSubmitPassword: Bool {
        let newCount = newPassword.count
        return !currentPassword.isEmpty
            && newCount >= 8
            && newCount <= 128
            && newPassword == confirmPassword
    }

    private func pickAndUploadAvatar() {
        let panel = NSOpenPanel()
        panel.canChooseFiles = true
        panel.canChooseDirectories = false
        panel.allowsMultipleSelection = false
        panel.allowedContentTypes = [.png, .jpeg, .webP]
        guard panel.runModal() == .OK, let url = panel.url else { return }

        isUploadingAvatar = true
        errorMessage = nil
        statusMessage = nil
        Task { @MainActor in
            defer { isUploadingAvatar = false }
            do {
                let loaded = try await AccountAvatarFileLoader.load(from: url)
                let client = try session.activeAPIClient()
                let updatedUser = try await client.uploadMyAvatar(
                    imageData: loaded.data,
                    contentType: loaded.contentType
                )
                session.updateCurrentUser(updatedUser)
                session.userAvatarStore.setUploadedImage(
                    NSImage(data: loaded.data),
                    userID: updatedUser.id,
                    updatedAt: updatedUser.avatarUpdatedAt
                )
                statusMessage = l10n.localized("settings.account.avatar_updated")
            } catch AccountAvatarLoadError.exceedsMaxSize {
                errorMessage = l10n.localized("settings.account.avatar_too_large")
            } catch AccountAvatarLoadError.emptyFile, AccountAvatarLoadError.unreadable {
                errorMessage = l10n.localized("settings.account.avatar_read_failed")
            } catch {
                errorMessage = session.localizedError(error)
            }
        }
    }

    private func removeAvatar() {
        isUploadingAvatar = true
        errorMessage = nil
        statusMessage = nil
        Task { @MainActor in
            defer { isUploadingAvatar = false }
            do {
                let client = try session.activeAPIClient()
                let updatedUser = try await client.deleteMyAvatar()
                session.updateCurrentUser(updatedUser)
                session.userAvatarStore.clear()
                statusMessage = l10n.localized("settings.account.avatar_removed")
            } catch {
                errorMessage = session.localizedError(error)
            }
        }
    }

    private func submitPasswordChange() {
        guard canSubmitPassword, !isChangingPassword else { return }
        isChangingPassword = true
        errorMessage = nil
        statusMessage = nil

        let cur = currentPassword
        let next = newPassword
        Task { @MainActor in
            defer { isChangingPassword = false }
            do {
                let client = try session.activeAPIClient()
                _ = try await client.changePassword(ChangePasswordRequest(currentPassword: cur, newPassword: next))
                currentPassword = ""
                newPassword = ""
                confirmPassword = ""
                statusMessage = l10n.localized("settings.account.password_updated")
            } catch {
                errorMessage = session.localizedError(error)
            }
        }
    }

    private func settingsCard<Content: View>(@ViewBuilder content: () -> Content) -> some View {
        content()
            .padding(16)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(FairyTheme.surfaceElevated, in: RoundedRectangle(cornerRadius: 12, style: .continuous))
            .overlay(
                RoundedRectangle(cornerRadius: 12, style: .continuous)
                    .strokeBorder(FairyTheme.hairlineSubtle, lineWidth: FairyTheme.hairlineWidth)
            )
    }
}
