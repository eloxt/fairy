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
    public let hostWindowProvider: () -> NSWindow?
    public let onConfirmSignOut: (Bool) -> Void

    @State private var currentPassword: String = ""
    @State private var newPassword: String = ""
    @State private var confirmPassword: String = ""
    @State private var isUploadingAvatar: Bool = false
    @State private var isChangingPassword: Bool = false
    @State private var statusMessage: String?
    @State private var errorMessage: String?

    public init(
        session: AppSessionController,
        hostWindowProvider: @escaping () -> NSWindow? = { NSApp.keyWindow },
        onConfirmSignOut: @escaping (Bool) -> Void
    ) {
        self.session = session
        self.hostWindowProvider = hostWindowProvider
        self.onConfirmSignOut = onConfirmSignOut
    }

    private var l10n: LanguageCoordinator {
        session.languageCoordinator
    }

    public var body: some View {
        Form {
            if let statusMessage, !statusMessage.isEmpty {
                Section {
                    Text(statusMessage)
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.semanticSuccess)
                }
            }

            if let errorMessage, !errorMessage.isEmpty {
                Section {
                    Text(errorMessage)
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.semanticDanger)
                }
            }

            Section {
                HStack(spacing: 14) {
                    avatarPreview

                    VStack(alignment: .leading, spacing: 4) {
                        HStack(alignment: .firstTextBaseline, spacing: 6) {
                            Text(displayName)
                                .font(FairyTheme.Typography.subhead15)
                                .foregroundStyle(FairyTheme.inkPrimary)
                                .lineLimit(1)
                                .truncationMode(.tail)

                            if let role = session.currentUser?.role {
                                Text("·")
                                    .font(FairyTheme.Typography.caption12)
                                    .foregroundStyle(FairyTheme.inkMuted)
                                    .accessibilityHidden(true)
                                Text(roleDisplayName(role))
                                    .font(FairyTheme.Typography.caption12)
                                    .foregroundStyle(FairyTheme.inkSecondary)
                                    .lineLimit(1)
                                    .truncationMode(.tail)
                                    .fixedSize(horizontal: true, vertical: false)
                            }
                        }

                        if let email = session.currentUser?.email {
                            Text(email)
                                .font(FairyTheme.Typography.caption12)
                                .foregroundStyle(FairyTheme.inkMuted)
                                .lineLimit(1)
                                .truncationMode(.tail)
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
                        .padding(.top, 2)
                    }

                    Spacer(minLength: 0)
                }
            }

            Section(l10n.localized("settings.account.change_password_title")) {
                passwordFieldRow(
                    label: l10n.localized("settings.account.current_password"),
                    text: $currentPassword
                )

                VStack(alignment: .trailing, spacing: 4) {
                    passwordFieldRow(
                        label: l10n.localized("settings.account.new_password"),
                        text: $newPassword,
                        isError: !newPassword.isEmpty && !(8...128).contains(newPassword.count)
                    )
                    if !newPassword.isEmpty && !(8...128).contains(newPassword.count) {
                        Text(l10n.localized("settings.account.password_length_error"))
                            .font(FairyTheme.Typography.micro11)
                            .foregroundStyle(FairyTheme.semanticDanger)
                    }
                }

                VStack(alignment: .trailing, spacing: 4) {
                    passwordFieldRow(
                        label: l10n.localized("settings.account.confirm_password"),
                        text: $confirmPassword,
                        isError: !confirmPassword.isEmpty && confirmPassword != newPassword
                    )
                    if !confirmPassword.isEmpty && confirmPassword != newPassword {
                        Text(l10n.localized("settings.account.password_mismatch_error"))
                            .font(FairyTheme.Typography.micro11)
                            .foregroundStyle(FairyTheme.semanticDanger)
                    }
                }

                HStack {
                    if !newPassword.isEmpty && !canSubmitPassword && (8...128).contains(newPassword.count) && (confirmPassword.isEmpty || confirmPassword == newPassword) {
                        Text(l10n.localized("settings.account.password_hint"))
                            .font(FairyTheme.Typography.micro11)
                            .foregroundStyle(FairyTheme.inkMuted)
                    }

                    Spacer(minLength: 0)

                    Button {
                        submitPasswordChange()
                    } label: {
                        Text(l10n.localized("settings.account.update_password_action"))
                            .fairyProminentButtonLabel()
                    }
                    .buttonStyle(.borderedProminent)
                    .tint((canSubmitPassword && !isChangingPassword) ? FairyTheme.accentPrimary : FairyTheme.disabledButtonBackground)
                    .disabled(!canSubmitPassword || isChangingPassword)
                }
            }

            Section(l10n.localized("settings.account.sessions_title")) {
                HStack(alignment: .center, spacing: 12) {
                    Text(l10n.localized("settings.account.sessions_note"))
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.inkMuted)
                        .fixedSize(horizontal: false, vertical: true)

                    Spacer(minLength: 8)

                    HStack(spacing: 8) {
                        Button(l10n.localized("settings.account.sign_out_device")) {
                            onConfirmSignOut(false)
                        }
                        .buttonStyle(.bordered)

                        Button(role: .destructive) {
                            onConfirmSignOut(true)
                        } label: {
                            Text(l10n.localized("settings.account.sign_out_all"))
                        }
                        .buttonStyle(.bordered)
                    }
                }
            }
        }
        .formStyle(.grouped)
        .fairySettingsGroupedSurface()
        .fairyNativeAccentGuard()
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
                    .frame(width: 52, height: 52)
                    .clipShape(Circle())
            } else {
                Circle()
                    .fill(FairyTheme.accentPrimary)
                    .frame(width: 52, height: 52)
                    .overlay(
                        Text(initial.isEmpty ? "F" : initial)
                            .font(.system(size: 20, weight: .semibold))
                            .foregroundStyle(FairyTheme.accentText)
                    )
            }
        }
        .overlay(
            Circle()
                .strokeBorder(FairyTheme.hairlineSubtle, lineWidth: FairyTheme.hairlineWidth)
        )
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
        isError: Bool = false
    ) -> some View {
        LabeledContent(label) {
            FairyPasswordField(
                placeholder: label,
                text: text,
                isError: isError,
                showLabel: l10n.localized("auth.password.show"),
                hideLabel: l10n.localized("auth.password.hide"),
                controlSize: .regular,
                hidesFieldLabel: true,
                onSubmit: {
                    if canSubmitPassword && !isChangingPassword {
                        submitPasswordChange()
                    }
                }
            )
            .frame(width: 240)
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

        let handlePanelResult: @MainActor (NSApplication.ModalResponse) -> Void = { response in
            guard response == .OK, let url = panel.url else { return }
            startAvatarUpload(from: url)
        }

        if let hostWindow = hostWindowProvider() {
            guard hostWindow.attachedSheet == nil else { return }
            panel.beginSheetModal(for: hostWindow) { response in
                Task { @MainActor in
                    handlePanelResult(response)
                }
            }
        } else {
            panel.begin { response in
                Task { @MainActor in
                    handlePanelResult(response)
                }
            }
        }
    }

    private func startAvatarUpload(from url: URL) {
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
}
